package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRelatedViewPortableFilterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slot, priorityKey, labelsKey, privateKey = "following", "delivery", "peer-priority", "peer-labels", "private-note"
	leaf := func(key, kind, operator, value string) store.CrossSpaceRelatedViewFilter {
		filter := store.CrossSpaceRelatedViewFilter{FieldKey: key, FieldKind: kind, Operator: operator}
		if value != "" {
			filter.Value = json.RawMessage(value)
		}
		return filter
	}
	secretEmpty := leaf(privateKey, "text", "is_empty", "")
	view := store.SpaceDetailRelatedView{ID: viewID, Name: "交付物", Columns: []store.SpaceRelatedViewColumn{{Kind: "title"}},
		Sources: []store.SpaceDetailRelatedViewSource{
			{ID: "urgent", Name: "加急交付", CrossSpaceFieldID: slot, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{Any: []store.CrossSpaceRelatedViewFilter{
				leaf(priorityKey, "select", "eq", `"加急"`), secretEmpty,
			}}},
			{ID: "review", Name: "待复核", CrossSpaceFieldID: slot, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{All: []store.CrossSpaceRelatedViewFilter{
				leaf(labelsKey, "multi_select", "contains", `"复核"`),
				leaf(labelsKey, "multi_select", "eq", `["复核","质量","质量"]`),
				leaf(priorityKey, "select", "ne", `"冻结"`),
			}}},
			{ID: "hidden", Name: "受限分支", CrossSpaceFieldID: slot, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{Any: []store.CrossSpaceRelatedViewFilter{
				secretEmpty, leaf(privateKey, "text", "ne", `"固定"`), leaf("missing-key", "text", "is_empty", ""),
				leaf(priorityKey, "number", "is_empty", ""),
			}}},
		},
	}
	sourceConfig := store.SpaceConfiguration{
		Revision: 1, Types: []store.SpaceType{{ID: "request", Key: "request", Name: "需求", DetailFormID: "details",
			CrossSpaceFields: []store.SpaceCrossSpaceField{{ID: slot, Name: "交付", Contexts: []string{"detail"}}}}},
		Forms: []store.SpaceForm{{ID: "details", Key: "details", Name: "详情", Context: "detail", TypeID: "request",
			DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "links", Name: "关联", RelatedViews: []store.SpaceDetailRelatedView{view}}}}}},
	}
	sourceSpace, err := repo.CreateSpace(ctx, admin, "过滤来源")
	must(t, err)
	peerSpace, err := repo.CreateSpace(ctx, admin, "两个对端项目定义")
	must(t, err)
	createProject := func(name, spaceID string, release int64) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: name, SpaceID: spaceID, SpaceReleaseRevision: release})
		must(t, err)
		_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "editor")
		must(t, err)
		return project
	}
	sourceRelease := publishAccessPolicyRelease(t, repo, admin, sourceSpace.ID, sourceConfig)
	source := createProject("需求项目", sourceSpace.ID, sourceRelease.Revision)
	peerDefinition := func(suffix string, revision int64) store.SpaceConfiguration {
		return store.SpaceConfiguration{
			Revision: revision,
			Types: []store.SpaceType{{ID: "delivery", Key: "delivery", Name: "交付物", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.SpaceFieldBinding{{FieldID: "priority-" + suffix}, {FieldID: "labels-" + suffix},
					{FieldID: "secret-" + suffix, ReadRoleIDs: []string{"reviewer"}}}}},
			Roles: []store.SpaceRole{{ID: "reviewer", Key: "reviewer", Name: "复核人"}},
			Fields: []store.SpaceField{
				{ID: "priority-" + suffix, Key: priorityKey, Name: "优先级", Kind: "select", Options: []store.Option{
					{ID: "rush-" + suffix, Label: "加急"}, {ID: "normal-" + suffix, Label: "一般"}, {ID: "hold-" + suffix, Label: "冻结"},
				}},
				{ID: "labels-" + suffix, Key: labelsKey, Name: "类型", Kind: "multi_select", Options: []store.Option{
					{ID: "review-" + suffix, Label: "复核"}, {ID: "qa-" + suffix, Label: "质量"},
					{ID: "qa-secondary-" + suffix, Label: "质量"},
				}},
				{ID: "secret-" + suffix, Key: privateKey, Name: "内部备注", Kind: "text"},
			},
		}
	}
	firstRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDefinition("north", 1))
	north := createProject("北区", peerSpace.ID, firstRelease.Revision)
	peerDraft, err := repo.SpaceDraft(ctx, admin, peerSpace.ID)
	must(t, err)
	secondRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDefinition("south", peerDraft.Revision))
	south := createProject("南区", peerSpace.ID, secondRelease.Revision)
	anchor, err := repo.CreateRecord(ctx, admin, source.ID, store.CreateRecordInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	asked, err := repo.CreateCrossSpaceRelation(ctx, admin, sourceSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "来源", Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, TypeID: "request"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err := repo.AcceptCrossSpaceRelation(ctx, admin, peerSpace.ID, asked.ID, asked.Revision)
	must(t, err)
	_, err = repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slot, RelationID: relation.ID}},
	})
	must(t, err)
	makePeer := func(project store.Project, suffix, title, priority, secret string, labels []string, added string) store.Record {
		t.Helper()
		valueOf := func(value any) json.RawMessage {
			raw, err := json.Marshal(value)
			must(t, err)
			return raw
		}
		values := map[string]json.RawMessage{"priority-" + suffix: valueOf(priority + "-" + suffix)}
		if labels != nil {
			for i := range labels {
				labels[i] += "-" + suffix
			}
			values["labels-"+suffix] = valueOf(labels)
		}
		if secret != "" {
			values["secret-"+suffix] = valueOf(secret)
		}
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title, Values: values}, "")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE records SET created_at=$1::timestamptz WHERE (tenant_id,project_id,id)=($2,$3,$4)`,
			"2025-01-"+added+"T00:00:00Z", admin.TenantID, project.ID, record.ID)
		must(t, err)
		return record
	}
	newestHidden := makePeer(north, "north", "不可从私有空值命中", "normal", "", nil, "08")
	a := makePeer(north, "north", "两个独立来源去重", "rush", "固定", []string{"review", "qa", "qa-secondary"}, "07")
	b := makePeer(south, "south", "相同标签不同标识", "rush", "固定", []string{"qa", "review", "qa-secondary"}, "06")
	c := makePeer(north, "north", "仅复核来源", "normal", "固定", []string{"review", "qa", "qa-secondary"}, "05")
	privileged := makePeer(south, "south", "不可从私有不等命中", "hold", "秘密", []string{"review", "qa", "qa-secondary"}, "04")
	for _, item := range []struct {
		project store.Project
		record  store.Record
	}{{north, newestHidden}, {north, a}, {south, b}, {north, c}, {south, privileged}} {
		edge, err := repo.CreateCrossSpaceRecordLink(ctx, admin, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: item.project.ID, TargetRecordID: item.record.ID,
		})
		must(t, err)
		if item.record.ID == newestHidden.ID {
			_, err := db.ExecContext(ctx, `UPDATE cross_space_record_links SET id='00000000-0000-4000-8000-000000000000' WHERE tenant_id=$1 AND id=$2`, admin.TenantID, edge.ID)
			must(t, err)
		}
	}

	read := func(actor store.Principal, cursor string, limit int) store.RecordRelatedViewPage {
		t.Helper()
		result, err := repo.ReadRecordRelatedView(ctx, actor, source.ID, anchor.ID, viewID, store.RecordPageQuery{Limit: limit, Cursor: cursor})
		must(t, err)
		return result
	}
	cursor := ""
	for i, want := range []store.Record{a, b, c} {
		page := read(member, cursor, 1)
		cursor = page.NextCursor
		wantSources := [][]string{{"urgent", "review"}, {"urgent"}, {"review"}}[i]
		if len(page.Items) != 1 || page.Items[0].RecordID != want.ID || !reflect.DeepEqual(page.Items[0].SourceIDs, wantSources) {
			t.Fatalf("filter or deduplication was applied after paging: %+v", page)
		}
		if (i < 2) != (cursor != "") {
			t.Fatalf("unexpected continuation after page %d: %+v", i+1, page)
		}
	}
	if page := read(admin, "", 10); len(page.Items) != 5 ||
		!reflect.DeepEqual(page.Items[0].SourceIDs, []string{"urgent", "hidden"}) ||
		!reflect.DeepEqual(page.Items[4].SourceIDs, []string{"hidden"}) {
		t.Fatalf("authorized private leaves did not affect independent sources correctly: %+v", page)
	}
	scoped := func(sourceID, cursor string, limit int) store.CrossSpaceLinkPage {
		t.Helper()
		result, err := repo.ListCrossSpaceRecordLinks(ctx, member, source.ID, anchor.ID,
			store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: cursor, Limit: limit})
		must(t, err)
		return result
	}
	first := scoped("urgent", "", 1)
	next := scoped("urgent", first.NextCursor, 1)
	if len(first.Items) != 1 || len(next.Items) != 1 || first.NextCursor == "" || next.NextCursor != "" ||
		!slices.Contains([]string{a.ID, b.ID}, first.Items[0].Record.ID) || !slices.Contains([]string{a.ID, b.ID}, next.Items[0].Record.ID) ||
		first.Items[0].Record.ID == next.Items[0].Record.ID {
		t.Fatalf("scoped link page did not filter both peers before LIMIT: %+v %+v", first, next)
	}
	if page := scoped("hidden", "", 10); len(page.Items) != 0 {
		t.Fatalf("a hidden, missing or incompatible field matched a scoped query: %+v", page)
	}
	raw, err := repo.ListCrossSpaceRecordLinks(ctx, member, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{Limit: 10})
	must(t, err)
	if len(raw.Items) != 5 {
		t.Fatalf("direct relation list incorrectly inherited view filters: %+v", raw)
	}
	detail, err := repo.RecordDetailForm(ctx, member, source.ID, anchor.ID)
	must(t, err)
	runtime, err := json.Marshal(detail.DetailLayout)
	must(t, err)
	if bytes.Contains(runtime, []byte(`"crossSpaceFilter"`)) {
		t.Fatalf("member detail form leaked authored filter: %s", runtime)
	}
	unlinked := makePeer(south, "south", "允许添加", "rush", "固定", nil, "03")
	blocked := makePeer(south, "south", "只在直接关系中出现", "hold", "", nil, "02")
	pick, err := repo.ListCrossSpaceLinkCandidates(ctx, member, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "urgent", Limit: 1})
	must(t, err)
	if len(pick.Items) != 1 || pick.Items[0].ID != unlinked.ID || pick.NextCursor != "" {
		t.Fatalf("view picker applied a different portable condition: %+v", pick)
	}
	direct, err := repo.ListCrossSpaceLinkCandidates(ctx, member, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Limit: 10})
	must(t, err)
	if !slices.ContainsFunc(direct.Items, func(record store.CrossSpaceRecordEndpoint) bool { return record.ID == blocked.ID }) {
		t.Fatalf("direct candidate mode incorrectly applied view conditions: %+v", direct)
	}

	scopes := []string{store.ApplicationScopeProjectsRead, store.ApplicationScopeWorkItemsRead}
	appDef, err := repo.CreateApplication(ctx, admin, store.CreateApplicationInput{Name: "关联条件读取应用", Scopes: scopes})
	must(t, err)
	appBinding, err := repo.InstallApplication(ctx, admin, store.InstallApplicationInput{ApplicationID: appDef.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []store.Project{source, north} {
		_, err = repo.SetApplicationProjectGrant(ctx, admin, appBinding.Installation.ID, project.ID, "viewer")
		must(t, err)
	}
	token, err := repo.IssueApplicationToken(ctx, appBinding.ClientID, appBinding.ClientSecret, scopes)
	must(t, err)
	app, err := repo.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	appPage := read(app, "", 1)
	if appPage.NextCursor == "" || len(appPage.Items) != 1 || appPage.Items[0].RecordID != a.ID ||
		!reflect.DeepEqual(appPage.Items[0].SourceIDs, []string{"urgent", "review"}) {
		t.Fatalf("app received a row or source derived from an unauthorized peer field: %+v", appPage)
	}
	if list := read(app, appPage.NextCursor, 1); len(list.Items) != 1 || list.Items[0].RecordID != c.ID || list.NextCursor != "" {
		t.Fatalf("app continuation includes rows outside its project grants: %+v", list)
	}
	must(t, repo.RemoveApplicationProjectGrant(ctx, admin, appBinding.Installation.ID, north.ID))
	_, err = repo.ReadRecordRelatedView(ctx, app, source.ID, anchor.ID, viewID, store.RecordPageQuery{Cursor: appPage.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if list := read(app, "", 10); len(list.Items) != 0 {
		t.Fatalf("app still receives filtered peer rows after project revocation: %+v", list)
	}

	beforeLabelChange := read(member, "", 1)
	peerDraft, err = repo.SpaceDraft(ctx, admin, peerSpace.ID)
	must(t, err)
	fieldIndex := slices.IndexFunc(peerDraft.Fields, func(field store.SpaceField) bool { return field.Key == priorityKey })
	optionIndex := slices.IndexFunc(peerDraft.Fields[fieldIndex].Options, func(option store.Option) bool { return option.Label == "加急" })
	peerDraft.Fields[fieldIndex].Options[optionIndex].Label = "优先处理"
	renamed := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDraft)
	southConfig, err := repo.Config(ctx, admin, south.ID)
	must(t, err)
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, south.ID, southConfig.Revision, renamed.Revision)
	must(t, err)
	_, err = repo.ReadRecordRelatedView(ctx, member, source.ID, anchor.ID, viewID, store.RecordPageQuery{Cursor: beforeLabelChange.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = repo.ListCrossSpaceRecordLinks(ctx, member, source.ID, anchor.ID,
		store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: "urgent", Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if refreshed := read(member, "", 10); len(refreshed.Items) != 2 || refreshed.Items[0].RecordID != a.ID || refreshed.Items[1].RecordID != c.ID {
		t.Fatalf("portable filter did not honor current peer option labels: %+v", refreshed)
	}
}
