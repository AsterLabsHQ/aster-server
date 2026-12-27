package crossspace_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewPortableFilterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slot, priorityKey, labelsKey, privateKey = "following", "delivery", "peer-priority", "peer-labels", "private-note"
	leaf := func(key, kind, operator, value string) crossspacemodel.CrossSpaceRelatedViewFilter {
		filter := crossspacemodel.CrossSpaceRelatedViewFilter{FieldKey: key, FieldKind: kind, Operator: operator}
		if value != "" {
			filter.Value = json.RawMessage(value)
		}
		return filter
	}
	secretEmpty := leaf(privateKey, "text", "is_empty", "")
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "交付物", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: "urgent", Name: "加急交付", CrossSpaceFieldID: slot, CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{Any: []crossspacemodel.CrossSpaceRelatedViewFilter{
				leaf(priorityKey, "select", "eq", `"加急"`), secretEmpty,
			}}},
			{ID: "review", Name: "待复核", CrossSpaceFieldID: slot, CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{All: []crossspacemodel.CrossSpaceRelatedViewFilter{
				leaf(labelsKey, "multi_select", "contains", `"复核"`),
				leaf(labelsKey, "multi_select", "eq", `["复核","质量","质量"]`),
				leaf(priorityKey, "select", "ne", `"冻结"`),
			}}},
			{ID: "hidden", Name: "受限分支", CrossSpaceFieldID: slot, CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{Any: []crossspacemodel.CrossSpaceRelatedViewFilter{
				secretEmpty, leaf(privateKey, "text", "ne", `"固定"`), leaf("missing-key", "text", "is_empty", ""),
				leaf(priorityKey, "number", "is_empty", ""),
			}}},
		},
	}
	sourceConfig := configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求", DetailFormID: "details",
			CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "交付", Contexts: []string{"detail"}}}}},
		Forms: []configmodel.ProjectForm{{ID: "details", Key: "details", Name: "详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "links", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}}}},
	}
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "过滤来源")
	must(t, err)
	peerSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "交付对端空间")
	must(t, err)
	createProject := func(name, spaceID string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: name, SpaceID: spaceID}, config)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project
	}
	source := createProject("需求项目", sourceSpace.ID, sourceConfig)
	peerDefinition := func(suffix string, revision int64) configmodel.ProjectDefinition {
		return configmodel.ProjectDefinition{
			Revision: revision,
			Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付物", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority-" + suffix}, {FieldID: "labels-" + suffix},
					{FieldID: "secret-" + suffix, ReadRoleIDs: []string{"reviewer"}}}}},
			Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "复核人"}},
			Fields: []configmodel.ProjectField{
				{ID: "priority-" + suffix, Key: priorityKey, Name: "优先级", Kind: "select", Options: []configmodel.Option{
					{ID: "rush-" + suffix, Label: "加急"}, {ID: "normal-" + suffix, Label: "一般"}, {ID: "hold-" + suffix, Label: "冻结"},
				}},
				{ID: "labels-" + suffix, Key: labelsKey, Name: "类型", Kind: "multi_select", Options: []configmodel.Option{
					{ID: "review-" + suffix, Label: "复核"}, {ID: "qa-" + suffix, Label: "质量"},
					{ID: "qa-secondary-" + suffix, Label: "质量"},
				}},
				{ID: "secret-" + suffix, Key: privateKey, Name: "内部备注", Kind: "text"},
			},
		}
	}
	// A relation connects two projects, so every linked delivery lives in the one peer project.
	north := createProject("北区", peerSpace.ID, peerDefinition("north", 1))
	anchor, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	asked, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), sourceSpace.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "来源", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: source.ID, TypeID: "request"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: north.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peerSpace.ID, asked.ID, asked.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slot, RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	makePeer := func(project definitionmodel.Project, suffix, title, priority, secret string, labels []string, added string) workitemmodel.Record {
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
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, Values: values}, "")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE records SET created_at=$1::timestamptz WHERE (tenant_id,project_id,id)=($2,$3,$4)`,
			"2025-01-"+added+"T00:00:00Z", admin.TenantID, project.ID, record.ID)
		must(t, err)
		return record
	}
	newestHidden := makePeer(north, "north", "不可从私有空值命中", "normal", "", nil, "08")
	a := makePeer(north, "north", "两个独立来源去重", "rush", "固定", []string{"review", "qa", "qa-secondary"}, "07")
	b := makePeer(north, "north", "相同标签不同标识", "rush", "固定", []string{"qa", "review", "qa-secondary"}, "06")
	c := makePeer(north, "north", "仅复核来源", "normal", "固定", []string{"review", "qa", "qa-secondary"}, "05")
	privileged := makePeer(north, "north", "不可从私有不等命中", "hold", "秘密", []string{"review", "qa", "qa-secondary"}, "04")
	for _, item := range []struct {
		project definitionmodel.Project
		record  workitemmodel.Record
	}{{north, newestHidden}, {north, a}, {north, b}, {north, c}, {north, privileged}} {
		edge, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: item.project.ID, TargetRecordID: item.record.ID,
		})
		must(t, err)
		if item.record.ID == newestHidden.ID {
			_, err := db.ExecContext(ctx, `UPDATE cross_space_record_links SET id='00000000-0000-4000-8000-000000000000' WHERE tenant_id=$1 AND id=$2`, admin.TenantID, edge.ID)
			must(t, err)
		}
	}

	read := func(actor testworld.Actor, cursor string, limit int) workitemmodel.RecordRelatedViewPage {
		t.Helper()
		result, err := world.WorkItems.ReadRecordRelatedView(ctx, workItemActor(actor), source.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Limit: limit, Cursor: cursor})
		must(t, err)
		return result
	}
	wanted := []struct {
		recordID string
		sources  []string
	}{
		{a.ID, []string{"urgent", "review"}},
		{b.ID, []string{"urgent"}},
		{c.ID, []string{"review"}},
	}
	cursor := ""
	for i, want := range wanted {
		page := read(member, cursor, 1)
		cursor = page.NextCursor
		if len(page.Items) != 1 || page.Items[0].RecordID != want.recordID || !reflect.DeepEqual(page.Items[0].SourceIDs, want.sources) {
			t.Fatalf("filter or deduplication was applied after paging: %+v", page)
		}
		if (i < len(wanted)-1) != (cursor != "") {
			t.Fatalf("unexpected continuation after page %d: %+v", i+1, page)
		}
	}
	if page := read(admin, "", 10); len(page.Items) != 5 ||
		!reflect.DeepEqual(page.Items[0].SourceIDs, []string{"urgent", "hidden"}) ||
		!reflect.DeepEqual(page.Items[4].SourceIDs, []string{"hidden"}) {
		t.Fatalf("authorized private leaves did not affect independent sources correctly: %+v", page)
	}
	scoped := func(sourceID, cursor string, limit int) crossspacemodel.CrossSpaceLinkPage {
		t.Helper()
		result, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(member), source.ID, anchor.ID,
			crossspacemodel.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: cursor, Limit: limit})
		must(t, err)
		return result
	}
	first := scoped("urgent", "", 1)
	next := scoped("urgent", first.NextCursor, 1)
	if len(first.Items) != 1 || len(next.Items) != 1 || first.NextCursor == "" || next.NextCursor != "" ||
		!slices.Contains([]string{a.ID, b.ID}, first.Items[0].Record.ID) || !slices.Contains([]string{a.ID, b.ID}, next.Items[0].Record.ID) ||
		first.Items[0].Record.ID == next.Items[0].Record.ID {
		t.Fatalf("scoped link page did not filter before LIMIT: %+v %+v", first, next)
	}
	if page := scoped("hidden", "", 10); len(page.Items) != 0 {
		t.Fatalf("a hidden, missing or incompatible field matched a scoped query: %+v", page)
	}
	raw, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(member), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{Limit: 10})
	must(t, err)
	if len(raw.Items) != 5 {
		t.Fatalf("direct relation list incorrectly inherited view filters: %+v", raw)
	}
	detail, err := world.WorkItems.RecordDetailForm(ctx, workItemActor(member), source.ID, anchor.ID)
	must(t, err)
	runtime, err := json.Marshal(detail.DetailLayout)
	must(t, err)
	if bytes.Contains(runtime, []byte(`"crossSpaceFilter"`)) {
		t.Fatalf("member detail form leaked authored filter: %s", runtime)
	}
	unlinked := makePeer(north, "north", "允许添加", "rush", "固定", nil, "03")
	blocked := makePeer(north, "north", "只在直接关系中出现", "hold", "", nil, "02")
	checkPicker := func() {
		t.Helper()
		pick, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(member), source.ID, anchor.ID, crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "urgent", Limit: 1})
		must(t, err)
		if len(pick.Items) != 1 || pick.Items[0].ID != unlinked.ID || pick.NextCursor != "" {
			t.Fatalf("view picker applied a different portable condition: %+v", pick)
		}
	}
	checkPicker()
	direct, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(member), source.ID, anchor.ID, crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Limit: 10})
	must(t, err)
	if !slices.ContainsFunc(direct.Items, func(record crossspacemodel.CrossSpaceRecordEndpoint) bool { return record.ID == blocked.ID }) {
		t.Fatalf("direct candidate mode incorrectly applied view conditions: %+v", direct)
	}

	scopes := []string{openplatformbiz.ApplicationScopeProjectsRead, openplatformbiz.ApplicationScopeWorkItemsRead}
	appDef, err := world.OpenPlatform.CreateApplication(ctx, actorSubject(admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "关联条件读取应用", Scopes: scopes})
	must(t, err)
	appBinding, err := world.OpenPlatform.InstallApplication(ctx, actorSubject(admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: appDef.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []definitionmodel.Project{source, north} {
		_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, appBinding.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
		must(t, err)
	}
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, appBinding.Installation.TenantID, appBinding.ClientID, appBinding.ClientSecret, scopes)
	must(t, err)
	app, err := resolveOpenPlatformTestPrincipal(ctx, world, token.AccessToken)
	must(t, err)
	appPage := read(app, "", 1)
	if appPage.NextCursor == "" || len(appPage.Items) != 1 || appPage.Items[0].RecordID != a.ID ||
		!reflect.DeepEqual(appPage.Items[0].SourceIDs, []string{"urgent", "review"}) {
		t.Fatalf("app received a row or source derived from an unauthorized peer field: %+v", appPage)
	}
	if list := read(app, appPage.NextCursor, 10); len(list.Items) != 2 || list.Items[0].RecordID != b.ID || list.Items[1].RecordID != c.ID ||
		list.NextCursor != "" {
		t.Fatalf("app continuation did not return the remaining granted rows: %+v", list)
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, appBinding.Installation.ID, north.ID))
	_, err = world.WorkItems.ReadRecordRelatedView(ctx, workItemActor(app), source.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: appPage.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if list := read(app, "", 10); len(list.Items) != 0 {
		t.Fatalf("app still receives filtered peer rows after project revocation: %+v", list)
	}

	beforeLabelChange := read(member, "", 1)
	peerDraft := readProjectDefinition(t, world, admin, north.ID)
	fieldIndex := slices.IndexFunc(peerDraft.Fields, func(field configmodel.ProjectField) bool { return field.Key == priorityKey })
	optionIndex := slices.IndexFunc(peerDraft.Fields[fieldIndex].Options, func(option configmodel.Option) bool { return option.Label == "加急" })
	peerDraft.Fields[fieldIndex].Options[optionIndex].Label = "优先处理"
	_, err = publishProjectDefinition(ctx, world.Definition, admin, north.ID, peerDraft)
	must(t, err)
	_, err = world.WorkItems.ReadRecordRelatedView(ctx, workItemActor(member), source.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: beforeLabelChange.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(member), source.ID, anchor.ID,
		crossspacemodel.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: "urgent", Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	// The peer revision invalidates cursors, while the same option ID still
	// selects the same records in the combined view, the source and its picker.
	refreshed := read(member, "", 10)
	if len(refreshed.Items) != len(wanted) || refreshed.NextCursor != "" {
		t.Fatalf("portable filter changed membership after a label edit: %+v", refreshed)
	}
	for i, want := range wanted {
		row := refreshed.Items[i]
		if row.RecordID != want.recordID || !slices.Equal(row.SourceIDs, want.sources) {
			t.Errorf("row %d after rename: got %s/%v, want %s/%v", i, row.RecordID, row.SourceIDs, want.recordID, want.sources)
		}
	}
	if links := scoped("urgent", "", 10); len(links.Items) != 2 || links.NextCursor != "" ||
		links.Items[0].Record.ID != first.Items[0].Record.ID || links.Items[1].Record.ID != next.Items[0].Record.ID {
		t.Errorf("renaming the option changed the scoped links: %+v", links)
	}
	checkPicker()
}
